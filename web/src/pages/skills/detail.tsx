import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { FilePlusIcon, FileTextIcon, HistoryIcon, RefreshCwIcon, Trash2Icon } from 'lucide-react'
import { useEffect, useRef, useState, type RefObject } from 'react'
import { Link, useBlocker, useNavigate, useParams } from 'react-router'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ItemAssignments } from '@/components/item-assignments'
import { PageHeader } from '@/components/page-header'
import { StatusDot } from '@/components/status-dot'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Textarea } from '@/components/ui/textarea'
import { api, ApiError } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { Skill, SkillFileInfo, SkillVersion } from '@/lib/types'
import { cn } from '@/lib/utils'
import { SOURCE_LABEL } from './list'

const fmtSize = (n: number) => (n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KiB` : `${(n / 1048576).toFixed(1)} MiB`)

/** Asks for an older version; nothing for the current one. */
const versionQuery = (sep: '?' | '&', old: string | null) => (old ? `${sep}version=${old}` : '')

/** Fetch one file. 415 means binary; surfaced as `binary: true` rather than an error. */
function useFile(id: string, path: string | null, currentHash: string, old: string | null) {
  const hash = old ?? currentHash
  return useQuery({
    queryKey: ['skill', id, 'file', path, hash],
    enabled: path != null,
    retry: false,
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[3] === path ? prev : undefined),
    queryFn: async () => {
      try {
        const r = await api.get<{ path: string; content: string }>(`/api/skills/${id}/file?path=${encodeURIComponent(path!)}${versionQuery('&', old)}`)
        return { binary: false, content: r.content }
      } catch (e) {
        if (e instanceof ApiError && e.status === 415) return { binary: true, content: '' }
        throw e
      }
    },
  })
}

function Editor({ skill, old, files, readOnly, leaving, unsaved }: { skill: Skill; /** The older version shown, null for the current one. */ old: string | null; files: SkillFileInfo[]; readOnly: boolean; leaving: RefObject<boolean>; /** Kept up to date with whether there are unsaved changes. */ unsaved: RefObject<boolean> }) {
  const qc = useQueryClient()
  const [path, setPath] = useState<string | null>(files.find((f) => f.path === 'SKILL.md')?.path ?? files[0]?.path ?? null)
  const [draft, setDraft] = useState<string | null>(null)
  const [newPath, setNewPath] = useState<string | null>(null)
  const file = useFile(skill.id, path, skill.currentHash, old)
  const original = file.data?.content ?? ''
  const dirty = draft !== null && draft !== original
  const text = draft ?? original
  useEffect(() => {
    unsaved.current = dirty
    return () => {
      unsaved.current = false
    }
  }, [dirty, unsaved])

  const blocker = useBlocker(() => dirty && !leaving.current)
  useEffect(() => {
    if (blocker.state !== 'blocked') return
    if (window.confirm('You have unsaved changes. Leave this page and discard them?')) blocker.proceed()
    else blocker.reset()
  }, [blocker])
  useEffect(() => {
    if (!dirty) return
    const h = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', h)
    return () => window.removeEventListener('beforeunload', h)
  }, [dirty])

  const refreshAll = () => {
    qc.invalidateQueries({ queryKey: ['skill', skill.id] })
    qc.invalidateQueries({ queryKey: ['skills'] })
  }
  const write = useMutation({
    mutationFn: (files: Record<string, string | null>) => api.put<Skill>(`/api/skills/${skill.id}/files`, { files }),
    onError: (e) => toast.error(`Couldn't save: ${e.message}`),
  })
  const select = (p: string) => {
    if (p === path || write.isPending) return
    if (dirty && !window.confirm('Discard unsaved changes to this file?')) return
    setDraft(null)
    setPath(p)
  }

  const save = () => {
    if (!path || !dirty || write.isPending) return
    write.mutate({ [path]: text }, { onSuccess: () => { toast.success(`Saved ${path}`); setDraft(null); refreshAll() } })
  }
  const addFile = () => {
    const p = (newPath ?? '').trim().replace(/^\/+/, '')
    if (!p) return
    if (files.some((f) => f.path === p)) return void toast.error(`${p} already exists`)
    write.mutate({ [p]: '' }, { onSuccess: () => { toast.success(`Added ${p}`); setNewPath(null); setDraft(null); setPath(p); refreshAll() } })
  }
  const removeFile = (p: string) =>
    write.mutate({ [p]: null }, { onSuccess: () => { toast.success(`Deleted ${p}`); setDraft(null); setPath('SKILL.md'); refreshAll() } })

  return (
    <div className="grid gap-4 md:grid-cols-[14rem_1fr]">
      <div className="space-y-2">
        <ul className="rounded-lg border p-1 text-sm">
          {files.map((f) => (
            <li key={f.path}>
              <button
                type="button"
                onClick={() => select(f.path)}
                className={cn('flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-accent', f.path === path && 'bg-accent font-medium')}
              >
                <FileTextIcon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                <span className="min-w-0 flex-1 truncate font-mono text-xs">{f.path}</span>
                <span className="shrink-0 text-xs text-muted-foreground">{fmtSize(f.size)}</span>
              </button>
            </li>
          ))}
        </ul>
        {!readOnly &&
          (newPath === null ? (
            <Button variant="outline" size="sm" className="w-full" onClick={() => setNewPath('')}><FilePlusIcon /> Add file</Button>
          ) : (
            <form className="flex gap-1" onSubmit={(e) => { e.preventDefault(); addFile() }}>
              <Input autoFocus value={newPath} onChange={(e) => setNewPath(e.target.value)} onKeyDown={(e) => e.key === 'Escape' && setNewPath(null)} placeholder="scripts/run.sh" className="h-8 font-mono text-xs" aria-label="New file path" />
              <Button type="submit" size="sm" disabled={write.isPending}>Add</Button>
            </form>
          ))}
      </div>
      <div className="min-w-0 space-y-2">
        <div className="flex min-h-8 items-center justify-between gap-2">
          <div className="flex items-center gap-2 font-mono text-sm">
            {path}
            {dirty && <Badge variant="outline" className="font-sans font-normal text-warning">Unsaved changes</Badge>}
          </div>
          {!readOnly && path && (
            <div className="flex items-center gap-2">
              {path !== 'SKILL.md' && (
                <ConfirmDialog
                  trigger={<Button variant="ghost" size="sm"><Trash2Icon /> Delete file</Button>}
                  title={`Delete ${path}?`}
                  description="The file is removed in a new version of this skill."
                  onConfirm={() => removeFile(path)}
                />
              )}
              <Button size="sm" disabled={!dirty || write.isPending} onClick={save}>{write.isPending ? 'Saving...' : 'Save'}</Button>
            </div>
          )}
        </div>
        {file.isPending ? (
          <Skeleton className="h-80 w-full" />
        ) : file.isError ? (
          <EmptyState title="Couldn't load file" description={file.error.message} />
        ) : file.data.binary ? (
          <EmptyState icon={FileTextIcon} title="Binary file, not editable" description="This file can't be shown as text." />
        ) : (
          <Textarea
            value={text}
            readOnly={readOnly}
            spellCheck={false}
            aria-label={`Contents of ${path}`}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === 's') {
                e.preventDefault()
                save()
              }
            }}
            className="h-96 resize-y font-mono text-xs leading-relaxed"
          />
        )}
        {!readOnly && <p className="text-xs text-muted-foreground">Ctrl/Cmd+S saves. Each save creates a new version that devices pick up on their next sync.</p>}
      </div>
    </div>
  )
}

function GitSource({ skill }: { skill: Skill }) {
  const qc = useQueryClient()
  const refresh = useMutation({
    mutationFn: () => api.post<Skill>(`/api/skills/${skill.id}/refresh`),
    onSuccess: (s) => {
      toast.success(s.currentHash === skill.currentHash ? 'Already up to date' : 'Updated from git')
      qc.invalidateQueries({ queryKey: ['skill', skill.id] })
      qc.invalidateQueries({ queryKey: ['skills'] })
    },
    onError: (e) => {
      toast.error(`Update failed: ${e.message}`)
      qc.invalidateQueries({ queryKey: ['skill', skill.id] })
    },
  })
  return (
    <section className="mb-6 space-y-3 rounded-lg border p-4">
      <div className="flex items-start justify-between gap-3">
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
          <dt className="text-muted-foreground">Repository</dt>
          <dd className="break-all font-mono text-xs">
            {skill.gitUrl}
            {skill.hasCredentials && <span className="ml-2 font-sans text-muted-foreground">private (token stored)</span>}
          </dd>
          <dt className="text-muted-foreground">Ref</dt>
          <dd className="font-mono text-xs">{skill.gitRef || 'default branch'}</dd>
          <dt className="text-muted-foreground">Path</dt>
          <dd className="font-mono text-xs">{skill.gitSubpath || '/'}</dd>
          <dt className="text-muted-foreground">Last checked</dt>
          <dd>{timeAgo(skill.lastCheckedAt)}</dd>
        </dl>
        <Button variant="outline" size="sm" disabled={refresh.isPending} onClick={() => refresh.mutate()}>
          <RefreshCwIcon className={cn(refresh.isPending && 'animate-spin')} /> {refresh.isPending ? 'Updating...' : 'Update now'}
        </Button>
      </div>
      {skill.lastError ? <StatusDot status="error" label={`Last check failed: ${skill.lastError}`} /> : skill.lastCheckedAt ? <StatusDot status="ok" label="Last check succeeded" /> : <StatusDot status="idle" label="Not checked since import" />}
      <p className="text-xs text-muted-foreground">Git skills are read-only here. Change them in the repository, then update.</p>
    </section>
  )
}

function Versions({ id, current, viewing, onView, readOnly }: { id: string; current: string; viewing: string | null; onView: (hash: string) => void; readOnly: boolean }) {
  const versions = useQuery({ queryKey: ['skill', id, 'versions'], queryFn: () => api.get<SkillVersion[]>(`/api/skills/${id}/versions`) })
  return (
    <section className="mt-8">
      <h2 className="mb-1 text-sm font-medium">Versions</h2>
      <p className="mb-2 text-xs text-muted-foreground">
        {readOnly ? 'This skill follows its repository. To stay on an older version, pin it on the device page.' : 'Open an older version to look at it or restore it. Devices can also be pinned to one on their page.'}
      </p>
      {versions.isPending ? (
        <Skeleton className="h-16 w-full" />
      ) : versions.isError ? (
        <p className="text-sm text-destructive">{versions.error.message}</p>
      ) : (
        <ul className="divide-y rounded-lg border text-sm">
          {versions.data.map((v) => (
            <li key={v.hash} className="flex items-center gap-3 px-3 py-2">
              <span className="font-mono text-xs">{v.hash.slice(0, 12)}</span>
              {v.hash === current && <Badge variant="outline" className="font-normal">Current</Badge>}
              <span className="ml-auto text-xs text-muted-foreground">{fmtSize(v.size)}</span>
              <span className="w-24 text-right text-xs text-muted-foreground">{timeAgo(v.createdAt)}</span>
              <span className="flex w-16 justify-end">
                {v.hash !== current && <Button variant="ghost" size="sm" className="h-7" disabled={v.hash === viewing} aria-label={`View version ${v.hash.slice(0, 12)}`} onClick={() => onView(v.hash)}>{v.hash === viewing ? 'Open' : 'View'}</Button>}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

export default function SkillDetailPage() {
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const skill = useQuery({ queryKey: ['skill', id], queryFn: () => api.get<Skill>(`/api/skills/${id}`), retry: false })
  const [old, setOld] = useState<string | null>(null) // an older version being viewed
  const hash = old ?? skill.data?.currentHash ?? ''
  const files = useQuery({ queryKey: ['skill', id, 'files', hash], enabled: !!skill.data, placeholderData: keepPreviousData, queryFn: () => api.get<SkillFileInfo[]>(`/api/skills/${id}/files${versionQuery('?', old)}`) })
  const leaving = useRef(false)
  const unsaved = useRef(false)
  const editor = useRef<HTMLDivElement>(null)
  const view = (h: string) => {
    if (unsaved.current && !window.confirm('Discard unsaved changes to this file?')) return
    setOld(h)
    editor.current?.scrollIntoView({ block: 'start' })
  }
  const restore = useMutation({
    mutationFn: (h: string) => api.post<Skill>(`/api/skills/${id}/restore`, { hash: h }),
    onSuccess: (s) => {
      qc.setQueryData(['skill', id], s)
      setOld(null)
      qc.invalidateQueries({ queryKey: ['skill', id] })
      qc.invalidateQueries({ queryKey: ['skills'] })
      toast.success('Restored version')
    },
    onError: (e) => toast.error(`Couldn't restore version: ${e.message}`),
  })
  const del = useMutation({
    mutationFn: () => api.del(`/api/skills/${id}`),
    onSuccess: () => {
      toast.success('Deleted skill')
      leaving.current = true
      qc.removeQueries({ queryKey: ['skill', id] })
      qc.invalidateQueries({ queryKey: ['skills'] })
      navigate('/skills', { replace: true })
    },
    onError: (e) => toast.error(`Couldn't delete: ${e.message}`),
  })

  if (skill.isPending) return <Skeleton className="h-64 w-full" />
  if (skill.isError) {
    const gone = skill.error instanceof ApiError && skill.error.status === 404
    return <EmptyState title={gone ? 'Skill not found' : "Couldn't load skill"} description={skill.error.message} action={<Button asChild variant="outline" size="sm"><Link to="/skills">Back to skills</Link></Button>} />
  }
  const s = skill.data
  const isGit = s.sourceType === 'git'
  return (
    <>
      <PageHeader
        title={s.name}
        description={
          <>
            {s.description || 'No description.'}{' '}
            <Badge variant="outline" className="ml-1 font-normal">{SOURCE_LABEL[s.sourceType] ?? s.sourceType}</Badge>
          </>
        }
        actions={
          <ConfirmDialog
            trigger={<Button variant="outline" size="sm"><Trash2Icon /> Delete</Button>}
            title={`Delete ${s.name}?`}
            description="The skill is removed from all devices on their next sync. This can't be undone."
            onConfirm={() => del.mutate()}
          />
        }
      />
      {isGit && <GitSource skill={s} />}
      <ItemAssignments kind="skill" id={s.id} name={s.name} />
      <div ref={editor} className="scroll-mt-4" />
      {old && (
        <div role="status" className="mb-4 flex flex-wrap items-center gap-2 rounded-lg border bg-muted/50 px-3 py-2 text-sm">
          <HistoryIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          <span className="mr-auto">Viewing older version <span className="font-mono text-xs">{old.slice(0, 12)}</span></span>
          <Button variant="outline" size="sm" onClick={() => setOld(null)}>Back to current</Button>
          {!isGit && <Button size="sm" disabled={restore.isPending} onClick={() => restore.mutate(old)}>{restore.isPending ? 'Restoring...' : 'Restore this version'}</Button>}
        </div>
      )}
      {files.isPending ? (
        <Skeleton className="h-96 w-full" />
      ) : files.isError ? (
        <EmptyState title="Couldn't load files" description={files.error.message} />
      ) : (
        <Editor key={`${s.id}:${old ?? ''}`} skill={s} old={old} files={files.data} readOnly={isGit || old !== null} leaving={leaving} unsaved={unsaved} />
      )}
      <Versions id={s.id} current={s.currentHash} viewing={old} onView={view} readOnly={isGit} />
    </>
  )
}
