import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { PencilIcon, Trash2Icon } from 'lucide-react'
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { toast } from 'sonner'
import { AssignmentMatrix } from '@/components/assignment-matrix'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { api, ApiError } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { Device, Profile } from '@/lib/types'

function RenameButton({ profile, onSave }: { profile: Profile; onSave: (name: string) => void }) {
  const [editing, setEditing] = useState(false)
  const [name, setName] = useState(profile.name)
  if (!editing) {
    return <Button variant="outline" size="sm" onClick={() => { setName(profile.name); setEditing(true) }}><PencilIcon /> Rename</Button>
  }
  const submit = () => {
    const n = name.trim()
    if (n && n !== profile.name) onSave(n)
    setEditing(false)
  }
  return (
    <form className="flex items-center gap-1" onSubmit={(e) => { e.preventDefault(); submit() }}>
      <Input autoFocus value={name} onChange={(e) => setName(e.target.value)} onKeyDown={(e) => e.key === 'Escape' && setEditing(false)} className="h-8 w-48" aria-label="Profile name" />
      <Button type="submit" size="sm">Save</Button>
      <Button type="button" size="sm" variant="ghost" onClick={() => setEditing(false)}>Cancel</Button>
    </form>
  )
}

export default function ProfileDetailPage() {
  const { id = '' } = useParams()
  const qc = useQueryClient()
  const nav = useNavigate()
  const profile = useQuery({ queryKey: ['profiles', id], queryFn: () => api.get<Profile>(`/api/profiles/${id}`) })
  const devices = useQuery({ queryKey: ['devices'], queryFn: () => api.get<Device[]>('/api/devices') })

  const rename = useMutation({
    mutationFn: (name: string) => api.patch<Profile>(`/api/profiles/${id}`, { name }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['profiles'] })
      toast.success('Renamed profile')
    },
    onError: (e) => toast.error(`Couldn't rename profile: ${e.message}`),
  })
  const remove = useMutation({
    mutationFn: () => api.del(`/api/profiles/${id}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['profiles'] })
      qc.invalidateQueries({ queryKey: ['devices'] })
      toast.success('Deleted profile')
      nav('/profiles')
    },
    onError: (e) => toast.error(`Couldn't delete profile: ${e.message}`),
  })

  if (profile.isPending) return <Skeleton className="h-64 w-full" />
  if (profile.isError) {
    return <EmptyState title={profile.error instanceof ApiError && profile.error.status === 404 ? 'Profile not found' : "Couldn't load profile"} description={profile.error.message} action={<Button asChild variant="outline"><Link to="/profiles">Back to profiles</Link></Button>} />
  }
  const p = profile.data
  const users = (devices.data ?? []).filter((d) => d.profileId === id)

  return (
    <>
      <PageHeader
        title={p.name}
        description="Items switched on here apply to every device using this profile. Devices can still override them."
        actions={
          <>
            <RenameButton profile={p} onSave={(n) => rename.mutate(n)} />
            <ConfirmDialog
              trigger={<Button variant="outline" size="sm"><Trash2Icon /> Delete</Button>}
              title={`Delete ${p.name}?`}
              description={p.deviceCount > 0 ? `${p.deviceCount} device(s) use this profile and will lose what it assigns on their next sync.` : 'Nothing uses this profile.'}
              onConfirm={() => remove.mutate()}
            />
          </>
        }
      />
      {rename.isError && <p role="alert" className="mb-4 text-sm text-destructive">Couldn't rename profile: {rename.error.message}</p>}
      <div className="space-y-8">
        <section className="space-y-3">
          <h2 className="text-sm font-medium">Assignments</h2>
          <AssignmentMatrix scope="profile" scopeId={id} />
        </section>
        <section className="space-y-3">
          <h2 className="text-sm font-medium">Devices using this profile</h2>
          {devices.isPending ? (
            <Skeleton className="h-12 w-full" />
          ) : devices.isError ? (
            <p role="alert" className="flex flex-wrap items-center gap-2 text-sm text-destructive">
              Couldn't load devices: {devices.error.message}
              <Button variant="outline" size="sm" onClick={() => devices.refetch()}>Try again</Button>
            </p>
          ) : users.length === 0 ? (
            <p className="text-sm text-muted-foreground">No device uses this profile yet. Pick it on a device page or when approving a device.</p>
          ) : (
            <ul className="divide-y rounded-lg border">
              {users.map((d) => (
                <li key={d.id} className="flex items-center justify-between gap-3 px-3 py-2 text-sm">
                  <Link to={`/devices/${d.id}`} className="font-medium hover:underline">{d.name}</Link>
                  <span className="text-muted-foreground">last seen {timeAgo(d.lastSeenAt)}</span>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </>
  )
}
